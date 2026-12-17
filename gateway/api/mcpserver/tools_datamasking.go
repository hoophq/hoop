package mcpserver

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/license"
	apigdatamasking "github.com/hoophq/hoop/gateway/api/datamasking"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/api/sidecarbind"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"gorm.io/gorm"
)

type datamaskingListInput struct{}

type datamaskingGetInput struct {
	ID string `json:"id" jsonschema:"data masking rule ID"`
}

type supportedEntityTypesEntry struct {
	Name        string   `json:"name" jsonschema:"entity type group name (e.g. presidio)"`
	EntityTypes []string `json:"entity_types" jsonschema:"list of entity type identifiers"`
}

type customEntityTypesEntry struct {
	Name     string   `json:"name" jsonschema:"custom entity type name"`
	Regex    string   `json:"regex,omitempty" jsonschema:"regex pattern for detection"`
	DenyList []string `json:"deny_list,omitempty" jsonschema:"list of denied values"`
	Score    float64  `json:"score,omitempty" jsonschema:"confidence score threshold"`
}

type datamaskingCreateInput struct {
	Name                 string                      `json:"name" jsonschema:"unique rule name"`
	Description          string                      `json:"description,omitempty" jsonschema:"human-readable description"`
	ConnectionIDs        []string                    `json:"connection_ids,omitempty" jsonschema:"UUIDs of the connections this rule applies to"`
	SupportedEntityTypes []supportedEntityTypesEntry `json:"supported_entity_types,omitempty" jsonschema:"built-in entity types to detect. Use a webapp preset key for round-trip with the UI: CONTACT_INFORMATION (EMAIL_ADDRESS, PHONE_NUMBER, PERSON), FINANCIAL_DATA (CREDIT_CARD, IBAN_CODE), NETWORK_IDENTIFIERS (IP_ADDRESS, URL), LOCATION_DATA, TIME_DATA, US_DOCUMENTS, UK_DOCUMENTS, EUROPEAN_DOCUMENTS, ASIA_PACIFIC_DOCUMENTS, MEDICAL_DATA, DEMOGRAPHIC_DATA, CRYPTO_IDENTIFIERS — or CUSTOM_SELECTION for an ad-hoc list. Names must be UPPERCASE."`
	CustomEntityTypes    []customEntityTypesEntry    `json:"custom_entity_types,omitempty" jsonschema:"custom entity type definitions. Each entry needs a UPPERCASE name and either a regex or a deny_list."`
	ScoreThreshold       *float64                    `json:"score_threshold,omitempty" jsonschema:"minimum confidence score for detection, between 0.0 and 1.0"`
	Attributes           []string                    `json:"attributes,omitempty" jsonschema:"connection attribute names this rule should apply to (scoping by attribute)"`
}

type datamaskingUpdateInput struct {
	ID                   string                      `json:"id" jsonschema:"data masking rule ID to update"`
	Description          string                      `json:"description,omitempty" jsonschema:"human-readable description"`
	ConnectionIDs        []string                    `json:"connection_ids,omitempty" jsonschema:"UUIDs of the connections this rule applies to"`
	SupportedEntityTypes []supportedEntityTypesEntry `json:"supported_entity_types,omitempty" jsonschema:"built-in entity types to detect. Use a webapp preset key for round-trip with the UI: CONTACT_INFORMATION (EMAIL_ADDRESS, PHONE_NUMBER, PERSON), FINANCIAL_DATA (CREDIT_CARD, IBAN_CODE), NETWORK_IDENTIFIERS (IP_ADDRESS, URL), LOCATION_DATA, TIME_DATA, US_DOCUMENTS, UK_DOCUMENTS, EUROPEAN_DOCUMENTS, ASIA_PACIFIC_DOCUMENTS, MEDICAL_DATA, DEMOGRAPHIC_DATA, CRYPTO_IDENTIFIERS — or CUSTOM_SELECTION for an ad-hoc list. Names must be UPPERCASE."`
	CustomEntityTypes    []customEntityTypesEntry    `json:"custom_entity_types,omitempty" jsonschema:"custom entity type definitions. Each entry needs a UPPERCASE name and either a regex or a deny_list."`
	ScoreThreshold       *float64                    `json:"score_threshold,omitempty" jsonschema:"minimum confidence score for detection, between 0.0 and 1.0"`
	Attributes           []string                    `json:"attributes,omitempty" jsonschema:"connection attribute names this rule should apply to (scoping by attribute)"`
}

type datamaskingDeleteInput struct {
	ID string `json:"id" jsonschema:"data masking rule ID to delete"`
}

func registerDataMaskingTools(server *mcp.Server) {
	openWorld := false

	mcp.AddTool(server, &mcp.Tool{
		Name:        "datamasking_rules_list",
		Description: "List all data masking rules configured for the organization",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}, datamaskingListHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "datamasking_rules_get",
		Description: "Get a single data masking rule by its ID",
		Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true, OpenWorldHint: &openWorld},
	}, datamaskingGetHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "datamasking_rules_create",
		Description: "Create a new data masking rule with entity type detection configuration",
		Annotations: &mcp.ToolAnnotations{OpenWorldHint: &openWorld},
	}, datamaskingCreateHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "datamasking_rules_update",
		Description: "Update an existing data masking rule by ID",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(true), OpenWorldHint: &openWorld},
	}, datamaskingUpdateHandler)

	mcp.AddTool(server, &mcp.Tool{
		Name:        "datamasking_rules_delete",
		Description: "Delete a data masking rule by ID. This action is irreversible",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: boolPtr(true), OpenWorldHint: &openWorld},
	}, datamaskingDeleteHandler)
}

func datamaskingListHandler(ctx context.Context, _ *mcp.CallToolRequest, _ datamaskingListInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}
	if !sc.IsAuditorOrAdminUser() {
		return errResult("admin or auditor access required"), nil, nil
	}

	rules, err := models.ListDataMaskingRules(sc.GetOrgID())
	if err != nil {
		return nil, nil, fmt.Errorf("failed listing data masking rules: %w", err)
	}
	targets, err := sidecarbind.LoadAll(models.DB, sc.GetOrgID(), services.SidecarRuleMask)
	if err != nil {
		return nil, nil, err
	}

	result := make([]map[string]any, 0, len(rules))
	for _, rule := range rules {
		result = append(result, datamaskingToMap(&rule, targets[rule.Name]))
	}
	return jsonResult(result)
}

func datamaskingGetHandler(ctx context.Context, _ *mcp.CallToolRequest, args datamaskingGetInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}
	if !sc.IsAuditorOrAdminUser() {
		return errResult("admin or auditor access required"), nil, nil
	}

	rule, err := models.GetDataMaskingRuleByID(sc.GetOrgID(), args.ID)
	if err == models.ErrNotFound {
		return errResult("data masking rule not found"), nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("failed fetching data masking rule: %w", err)
	}
	targets, err := sidecarbind.Load(models.DB, sc.GetOrgID(), services.SidecarRuleMask, rule.Name)
	if err != nil {
		return nil, nil, err
	}

	return jsonResult(datamaskingToMap(rule, targets))
}

func datamaskingCreateHandler(ctx context.Context, _ *mcp.CallToolRequest, args datamaskingCreateInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}
	if !sc.IsAdminUser() {
		return errResult("admin access required"), nil, nil
	}
	if err := services.CheckRedactProvider(); err != nil {
		return errResult(err.Error()), nil, nil
	}

	supported := toModelSupportedEntityTypes(args.SupportedEntityTypes)
	custom := toModelCustomEntityTypes(args.CustomEntityTypes)
	connectionIDs := filterEmptyStrings(args.ConnectionIDs)
	payload := apigdatamasking.RulePayload{
		SupportedEntityTypes: supported,
		CustomEntityTypes:    custom,
		ScoreThreshold:       args.ScoreThreshold,
		ConnectionIDs:        connectionIDs,
	}
	if err := apigdatamasking.ValidateRulePayload(payload); err != nil {
		return errResult(err.Error()), nil, nil
	}

	if sc.GetLicenseType() == license.OSSType {
		counted, err := apigdatamasking.CountedOSSRules(sc.GetOrgID(), "")
		if err != nil {
			return nil, nil, fmt.Errorf("failed listing data masking rules: %w", err)
		}
		if counted >= 1 {
			return errResult("data masking rules are limited to 1 rule in the OSS version"), nil, nil
		}
		if err := apigdatamasking.ValidateOSSLimits(payload); err != nil {
			return errResult(err.Error()), nil, nil
		}
	}

	rule := &models.DataMaskingRule{
		ID:                   uuid.NewString(),
		OrgID:                sc.GetOrgID(),
		Name:                 args.Name,
		Description:          args.Description,
		SupportedEntityTypes: supported,
		CustomEntityTypes:    custom,
		ScoreThreshold:       args.ScoreThreshold,
		ConnectionIDs:        connectionIDs,
		UpdatedAt:            time.Now().UTC(),
	}

	// The lock order of a mask rule write (services.maskLockTx), as the REST
	// route takes it.
	err := sidecarbind.Transaction(models.DB, func(tx *gorm.DB) error {
		if err := sidecarbind.LockMaskRuleTx(tx, sc.GetOrgID(), "", nil, connectionIDs); err != nil {
			return err
		}
		return models.CreateDataMaskingRuleTx(tx, rule)
	})
	resp := rule
	if err == models.ErrAlreadyExists {
		return errResult("data masking rule already exists"), nil, nil
	}
	if err == models.ErrNotFound {
		return errResult("connection not found: a connection reference in the connection_ids field does not exist"), nil, nil
	}
	if err == sidecarbind.ErrBindingsMoved {
		return errResult(err.Error()), nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("failed creating data masking rule: %w", err)
	}

	if len(args.Attributes) > 0 {
		orgID, parseErr := uuid.Parse(sc.GetOrgID())
		if parseErr != nil {
			return nil, nil, fmt.Errorf("invalid org id: %w", parseErr)
		}
		if err := models.UpsertDatamaskingRuleAttributes(models.DB, orgID, resp.Name, args.Attributes); err != nil {
			return nil, nil, fmt.Errorf("failed upserting data masking rule attributes: %w", err)
		}
		resp.Attributes = args.Attributes
	}

	return jsonResult(datamaskingToMap(resp, nil))
}

func datamaskingUpdateHandler(ctx context.Context, _ *mcp.CallToolRequest, args datamaskingUpdateInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}
	if !sc.IsAdminUser() {
		return errResult("admin access required"), nil, nil
	}

	existing, err := models.GetDataMaskingRuleByID(sc.GetOrgID(), args.ID)
	if err == models.ErrNotFound {
		return errResult("data masking rule not found"), nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("failed fetching data masking rule: %w", err)
	}
	if msg := ruleOwnerRefusal(sc.GetOrgID(), existing.ManagedBy, existing.RulepackID, "modified"); msg != "" {
		return errResult(msg), nil, nil
	}

	supported := toModelSupportedEntityTypes(args.SupportedEntityTypes)
	custom := toModelCustomEntityTypes(args.CustomEntityTypes)
	connectionIDs := filterEmptyStrings(args.ConnectionIDs)
	payload := apigdatamasking.RulePayload{
		SupportedEntityTypes: supported,
		CustomEntityTypes:    custom,
		ScoreThreshold:       args.ScoreThreshold,
		ConnectionIDs:        connectionIDs,
	}
	if err := apigdatamasking.ValidateRulePayload(payload); err != nil {
		return errResult(err.Error()), nil, nil
	}
	if sc.GetLicenseType() == license.OSSType {
		if err := apigdatamasking.ValidateOSSLimits(payload); err != nil {
			return errResult(err.Error()), nil, nil
		}
		// An edit that turns an uncounted default into the admin's own rule
		// must fit the limit, as a new rule must (the REST Put holds the same).
		if services.IsUnchangedDefaultMask(existing) && !services.IsUnchangedDefaultMask(&models.DataMaskingRule{
			Name: existing.Name, SidecarSpec: existing.SidecarSpec, ScoreThreshold: args.ScoreThreshold,
			SupportedEntityTypes: supported, CustomEntityTypes: custom,
		}) {
			counted, err := apigdatamasking.CountedOSSRules(sc.GetOrgID(), existing.ID)
			if err != nil {
				return nil, nil, fmt.Errorf("failed listing data masking rules: %w", err)
			}
			if counted >= 1 {
				return errResult("data masking rules are limited to 1 rule in the OSS version"), nil, nil
			}
		}
	}
	attributes := []string(existing.Attributes)
	if args.Attributes != nil {
		attributes = args.Attributes
	}
	if err := apigdatamasking.RedactProviderError(existing.SidecarSpec, connectionIDs, attributes); err != nil {
		return errResult(err.Error()), nil, nil
	}

	// No name: this tool does not rename, and the update keeps the stored one.
	rule := &models.DataMaskingRule{
		ID:                   args.ID,
		OrgID:                sc.GetOrgID(),
		Description:          args.Description,
		SupportedEntityTypes: supported,
		CustomEntityTypes:    custom,
		ScoreThreshold:       args.ScoreThreshold,
		SidecarSpec:          existing.SidecarSpec,
		RulepackID:           existing.RulepackID,
		ConnectionIDs:        connectionIDs,
		UpdatedAt:            time.Now().UTC(),
	}

	err = sidecarbind.Transaction(models.DB, func(tx *gorm.DB) error {
		rule.Name = "" // the update fills it from the row
		if err := sidecarbind.LockMaskRuleTx(tx, sc.GetOrgID(), args.ID, nil, connectionIDs); err != nil {
			return err
		}
		return models.UpdateDataMaskingRuleTx(tx, rule)
	})
	resp := rule
	if err == models.ErrNotFound {
		return errResult("data masking rule not found"), nil, nil
	}
	if err == sidecarbind.ErrBindingsMoved {
		return errResult(err.Error()), nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("failed updating data masking rule: %w", err)
	}

	if args.Attributes != nil {
		orgID, parseErr := uuid.Parse(sc.GetOrgID())
		if parseErr != nil {
			return nil, nil, fmt.Errorf("invalid org id: %w", parseErr)
		}
		if err := models.UpsertDatamaskingRuleAttributes(models.DB, orgID, resp.Name, args.Attributes); err != nil {
			return nil, nil, fmt.Errorf("failed upserting data masking rule attributes: %w", err)
		}
		resp.Attributes = args.Attributes
	}
	targets, err := sidecarbind.Load(models.DB, sc.GetOrgID(), services.SidecarRuleMask, resp.Name)
	if err != nil {
		return nil, nil, err
	}

	return jsonResult(datamaskingToMap(resp, targets))
}

func datamaskingDeleteHandler(ctx context.Context, _ *mcp.CallToolRequest, args datamaskingDeleteInput) (*mcp.CallToolResult, any, error) {
	sc := storageContextFrom(ctx)
	if sc == nil {
		return nil, nil, fmt.Errorf("unauthorized: missing auth context")
	}
	if !sc.IsAdminUser() {
		return errResult("admin access required"), nil, nil
	}

	existing, err := models.GetDataMaskingRuleByID(sc.GetOrgID(), args.ID)
	if err == models.ErrNotFound {
		return errResult("data masking rule not found"), nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("failed fetching data masking rule: %w", err)
	}
	if msg := ruleOwnerRefusal(sc.GetOrgID(), existing.ManagedBy, existing.RulepackID, "deleted"); msg != "" {
		return errResult(msg), nil, nil
	}

	err = sidecarbind.Transaction(models.DB, func(tx *gorm.DB) error {
		if err := sidecarbind.LockMaskRuleTx(tx, sc.GetOrgID(), args.ID, nil, nil); err != nil {
			return err
		}
		return models.DeleteDataMaskingRuleTx(tx, sc.GetOrgID(), args.ID)
	})
	switch err {
	case models.ErrNotFound:
		return errResult("data masking rule not found"), nil, nil
	case sidecarbind.ErrBindingsMoved:
		return errResult(err.Error()), nil, nil
	case nil:
		return textResult(fmt.Sprintf("data masking rule %q deleted successfully", args.ID)), nil, nil
	default:
		return nil, nil, fmt.Errorf("failed deleting data masking rule: %w", err)
	}
}

func datamaskingToMap(rule *models.DataMaskingRule, targets []openapi.SidecarRuleTarget) map[string]any {
	m := map[string]any{
		"id":          rule.ID,
		"name":        rule.Name,
		"description": rule.Description,
		"updated_at":  rule.UpdatedAt,
	}
	if len(rule.SupportedEntityTypes) > 0 {
		m["supported_entity_types"] = rule.SupportedEntityTypes
	}
	if len(rule.CustomEntityTypes) > 0 {
		m["custom_entity_types"] = rule.CustomEntityTypes
	}
	if rule.ScoreThreshold != nil {
		m["score_threshold"] = *rule.ScoreThreshold
	}
	if len(rule.ConnectionIDs) > 0 {
		m["connection_ids"] = rule.ConnectionIDs
	}
	if len(rule.Attributes) > 0 {
		m["attributes"] = rule.Attributes
	}
	addSidecarFields(m, rule.SidecarSpec, targets)
	return m
}

func toModelSupportedEntityTypes(entries []supportedEntityTypesEntry) models.SupportedEntityTypesList {
	if len(entries) == 0 {
		return nil
	}
	result := make(models.SupportedEntityTypesList, len(entries))
	for i, e := range entries {
		result[i] = models.SupportedEntityTypesEntry{
			Name:        e.Name,
			EntityTypes: e.EntityTypes,
		}
	}
	return result
}

func toModelCustomEntityTypes(entries []customEntityTypesEntry) models.CustomEntityTypesList {
	if len(entries) == 0 {
		return nil
	}
	result := make(models.CustomEntityTypesList, len(entries))
	for i, e := range entries {
		result[i] = models.CustomEntityTypesEntry{
			Name:     e.Name,
			Regex:    e.Regex,
			DenyList: e.DenyList,
			Score:    e.Score,
		}
	}
	return result
}
