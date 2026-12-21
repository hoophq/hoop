package apigdatamasking

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/hoophq/hoop/common/featureflag"
	"github.com/hoophq/hoop/common/license"
	"github.com/hoophq/hoop/common/log"
	"github.com/hoophq/hoop/gateway/api/httputils"
	"github.com/hoophq/hoop/gateway/api/openapi"
	"github.com/hoophq/hoop/gateway/api/sidecarbind"
	"github.com/hoophq/hoop/gateway/audit"
	"github.com/hoophq/hoop/gateway/models"
	"github.com/hoophq/hoop/gateway/services"
	"github.com/hoophq/hoop/gateway/storagev2"
	"gorm.io/gorm"
)

// requireRedactProvider aborts a rule write with 422 when the rule needs the
// server's DLP provider and none is configured (the invariant and remediation
// text live in services.CheckRedactProvider). A rule needs it when it binds
// gateway targets (connections or attributes), or when it carries no sidecar
// spec at all; a rule that only a sidecar runs masks in-process and needs
// none. Read/list/delete stay available so existing rules remain visible and
// removable.
func requireRedactProvider(c *gin.Context, req *openapi.DataMaskingRuleRequest, spec json.RawMessage) bool {
	if err := RedactProviderError(spec, req.ConnectionIDs, req.Attributes); err != nil {
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": err.Error()})
		return false
	}
	return true
}

func RedactProviderError(spec json.RawMessage, connectionIDs, attributes []string) error {
	sidecarOnly := len(spec) > 0 && string(spec) != "null" &&
		len(connectionIDs) == 0 && len(attributes) == 0
	if sidecarOnly {
		return nil
	}
	return services.CheckRedactProvider()
}

func getLicenseType(ctx *storagev2.Context) string {
	licenseType := license.OSSType
	if ctx.OrgLicenseData != nil && len(*ctx.OrgLicenseData) > 0 {
		var l license.License
		err := json.Unmarshal(*ctx.OrgLicenseData, &l)
		if err == nil {
			licenseType = l.Payload.Type
		}
	}

	return licenseType
}

// RulePayload is the validation-relevant subset of a data masking rule. It is the
// shared shape consumed by ValidateRulePayload and ValidateOSSLimits so both the HTTP
// API and the MCP server can run identical input checks.
type RulePayload struct {
	SupportedEntityTypes []models.SupportedEntityTypesEntry
	CustomEntityTypes    []models.CustomEntityTypesEntry
	ScoreThreshold       *float64
	ConnectionIDs        []string
}

func rulePayloadFromRequest(req *openapi.DataMaskingRuleRequest) RulePayload {
	supportedEntityTypes := make([]models.SupportedEntityTypesEntry, len(req.SupportedEntityTypes))
	for i, entityType := range req.SupportedEntityTypes {
		supportedEntityTypes[i] = models.SupportedEntityTypesEntry{
			Name:        entityType.Name,
			EntityTypes: entityType.EntityTypes,
		}
	}
	customEntityTypes := make([]models.CustomEntityTypesEntry, len(req.CustomEntityTypesEntrys))
	for i, entityType := range req.CustomEntityTypesEntrys {
		customEntityTypes[i] = models.CustomEntityTypesEntry{
			Name:     entityType.Name,
			Regex:    entityType.Regex,
			DenyList: entityType.DenyList,
			Score:    entityType.Score,
		}
	}
	return RulePayload{
		SupportedEntityTypes: supportedEntityTypes,
		CustomEntityTypes:    customEntityTypes,
		ScoreThreshold:       req.ScoreThreshold,
		ConnectionIDs:        req.ConnectionIDs,
	}
}

func validateSupportedEntityTypes(name string, entityTypes []string) error {
	if len(entityTypes) == 0 || name == "" {
		return fmt.Errorf("missing entity types or name in supported entity types")
	}
	if name != strings.ToUpper(name) {
		return fmt.Errorf("entity type name must be uppercase: %s", name)
	}
	for _, entityType := range entityTypes {
		if !isCanonicalEntityType(entityType) {
			return fmt.Errorf("entity type must contain only uppercase letters, digits, or underscores: %q", entityType)
		}
	}
	return nil
}

func isCanonicalEntityType(entityType string) bool {
	if entityType == "" {
		return false
	}
	for i := 0; i < len(entityType); i++ {
		c := entityType[i]
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// ValidateRulePayload runs the field-level checks the HTTP API enforces on data
// masking rule create/update requests: score range, connection ID format, entity-type
// name shape, and required regex/deny_list/name on custom entries. Independent of
// license type — call ValidateOSSLimits separately for OSS gating.
func ValidateRulePayload(p RulePayload) error {
	if p.ScoreThreshold != nil &&
		(math.IsNaN(*p.ScoreThreshold) || math.IsInf(*p.ScoreThreshold, 0) ||
			*p.ScoreThreshold < 0 || *p.ScoreThreshold > 1) {
		return fmt.Errorf("score threshold must be between 0 and 1")
	}
	for _, connID := range p.ConnectionIDs {
		if _, err := uuid.Parse(connID); err != nil {
			return fmt.Errorf("invalid connection ID %s", connID)
		}
	}
	for _, e := range p.SupportedEntityTypes {
		if err := validateSupportedEntityTypes(e.Name, e.EntityTypes); err != nil {
			return err
		}
	}
	for _, e := range p.CustomEntityTypes {
		if e.Name == "" || (len(e.DenyList) == 0 && e.Regex == "") {
			return fmt.Errorf("missing name, deny_list or regex in custom entity types")
		}
		if e.Name != strings.ToUpper(e.Name) {
			return fmt.Errorf("entity type name must be uppercase: %s", e.Name)
		}
	}
	return nil
}

// ValidateOSSLimits enforces the OSS-license caps on a data masking rule payload.
// Callers should run this only when the org is on the OSS license.
func ValidateOSSLimits(p RulePayload) error {
	if len(p.SupportedEntityTypes) > 0 && len(p.CustomEntityTypes) > 0 {
		return fmt.Errorf("supported entity types and custom entity types cannot be both defined in OSS version")
	}
	if len(p.SupportedEntityTypes) > 1 {
		return fmt.Errorf("supported entity types are limited to 1 rule in OSS version")
	}
	if len(p.SupportedEntityTypes) > 0 && len(p.SupportedEntityTypes[0].EntityTypes) > 1 {
		return fmt.Errorf("supported entity types are limited to 1 entity type in OSS version")
	}
	if len(p.CustomEntityTypes) > 1 {
		return fmt.Errorf("custom entity types are limited to 1 rule in OSS version")
	}
	if len(p.CustomEntityTypes) > 0 {
		if len(p.CustomEntityTypes[0].DenyList) > 1 {
			return fmt.Errorf("custom entity types deny list is limited to 1 entry in OSS version")
		}
		if len(p.CustomEntityTypes[0].Regex) > 0 && len(p.CustomEntityTypes[0].DenyList) > 0 {
			return fmt.Errorf("custom entity types cannot have both regex and deny list in OSS version")
		}
	}
	return nil
}

// CountedOSSRules counts the org's data masking rules the OSS limit counts:
// not a rulepack's, not an unedited catalog default (the plane added it, not
// the admin), and not the rule exceptID.
func CountedOSSRules(orgID, exceptID string) (int, error) {
	rules, err := models.ListDataMaskingRules(orgID)
	if err != nil {
		return 0, err
	}
	rules = slices.DeleteFunc(rules, func(r models.DataMaskingRule) bool {
		return r.ID == exceptID || services.IsUnchangedDefaultMask(&r)
	})
	return len(rules), nil
}

// validateOssRulesLimitations enforces the OSS-license caps on the openapi-shaped
// HTTP request. Keep in sync with ValidateOSSLimits, which mirrors these checks for
// callers that work with model types (e.g. the MCP server).
func validateOssRulesLimitations(req *openapi.DataMaskingRuleRequest) error {
	if len(req.SupportedEntityTypes) > 0 && len(req.CustomEntityTypesEntrys) > 0 {
		return fmt.Errorf("supported entity types and custom entity types cannot be both defined in OSS version")
	}

	if len(req.SupportedEntityTypes) > 1 {
		return fmt.Errorf("supported entity types are limited to 1 rule in OSS version")
	}
	if len(req.SupportedEntityTypes) > 0 && len(req.SupportedEntityTypes[0].EntityTypes) > 1 {
		return fmt.Errorf("supported entity types are limited to 1 entity type in OSS version")
	}

	if len(req.CustomEntityTypesEntrys) > 1 {
		return fmt.Errorf("custom entity types are limited to 1 rule in OSS version")
	}
	if len(req.CustomEntityTypesEntrys) > 0 {
		if len(req.CustomEntityTypesEntrys[0].DenyList) > 1 {
			return fmt.Errorf("custom entity types deny list is limited to 1 entry in OSS version")
		}
		if len(req.CustomEntityTypesEntrys[0].Regex) > 0 && len(req.CustomEntityTypesEntrys[0].DenyList) > 0 {
			return fmt.Errorf("custom entity types cannot have both regex and deny list in OSS version")
		}
	}

	return nil
}

// CreateDataMaskingRule
//
//	@Summary		Create Data Masking Rule
//	@Description	Create Data Masking Rule
//	@Tags			Data Masking Rules
//	@Accept			json
//	@Produce		json
//	@Param			request			body		openapi.DataMaskingRuleRequest	true	"The request body resource"
//	@Success		201				{object}	openapi.DataMaskingRule
//	@Failure		400,409,422,500	{object}	openapi.HTTPError
//	@Router			/datamasking-rules [post]
func Post(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	req, payload := parseRequestPayload(c)
	if req == nil {
		return
	}
	if !requireRedactProvider(c, req, req.SidecarSpec) {
		return
	}

	licenseType := getLicenseType(ctx)
	if licenseType == license.OSSType {
		counted, err := CountedOSSRules(ctx.GetOrgID(), "")
		if err != nil {
			httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed listing data masking rules: %v", err)
			return
		}

		if counted >= 1 {
			c.JSON(http.StatusForbidden, gin.H{"message": "data masking rules are limited to 1 rule in OSS version"})
			return
		}

		if err := validateOssRulesLimitations(req); err != nil {
			c.JSON(http.StatusForbidden, gin.H{"message": err.Error()})
			return
		}
	}

	supportedEntityTypes := payload.SupportedEntityTypes
	customEntityTypes := payload.CustomEntityTypes

	if sidecarbind.Refuse(c, ctx.GetOrgID(), sidecarbind.Request{
		Kind: services.SidecarRuleMask, Name: req.Name, StoredName: "",
		Spec: req.SidecarSpec, Targets: req.SidecarTargets,
	}) {
		return
	}

	rule := &models.DataMaskingRule{
		ID:                   uuid.NewString(),
		OrgID:                ctx.OrgID,
		Name:                 req.Name,
		Description:          req.Description,
		SupportedEntityTypes: supportedEntityTypes,
		CustomEntityTypes:    customEntityTypes,
		ScoreThreshold:       req.ScoreThreshold,
		SidecarSpec:          req.SidecarSpec,
		ConnectionIDs:        req.ConnectionIDs,
		UpdatedAt:            time.Now().UTC(),
	}
	// One transaction: the rule, its attributes and its sidecar bindings. A
	// binding that fails after the rule row commits leaves the OLD bindings
	// serving the NEW spec, which is the pairing sidecarbind.Refuse rejects.
	var attrErr, bindErr error
	err := sidecarbind.Transaction(models.DB, func(tx *gorm.DB) error {
		attrErr, bindErr = nil, nil
		// The sidecars' rows, then the mask lock: the lock order
		// (services.maskLockTx).
		if err := sidecarbind.LockMaskRuleTx(tx, ctx.GetOrgID(), "", req.SidecarTargets, req.ConnectionIDs); err != nil {
			return err
		}
		if err := models.CreateDataMaskingRuleTx(tx, rule); err != nil {
			return err
		}
		if attrErr = upsertDatamaskingRuleAttributes(tx, ctx, req.Name, req.Attributes); attrErr != nil {
			return attrErr
		}
		bindErr = sidecarbind.PersistTx(tx, ctx.GetOrgID(), services.SidecarRuleMask, rule.Name, req.SidecarTargets)
		return bindErr
	})
	evt := audit.NewEvent(audit.ResourceDataMasking, audit.ActionCreate).
		Resource("", req.Name).
		Set("name", req.Name).
		Set("description", req.Description).
		Set("supported_entity_types", supportedEntityTypes).
		Set("custom_entity_types", customEntityTypes).
		Set("score_threshold", req.ScoreThreshold).
		Set("connection_ids", req.ConnectionIDs).
		Set("attributes", req.Attributes)
	defer func() { evt.Log(c) }()

	evt.Resource(rule.ID, req.Name)
	evt.Err(err)
	switch {
	case attrErr != nil:
		httputils.AbortWithErr(c, http.StatusInternalServerError, attrErr, "Failed upserting data masking rule attributes: %v", attrErr)
		return
	case bindErr != nil && services.IsBindingRefusal(bindErr):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": bindErr.Error()})
		return
	case bindErr != nil:
		httputils.AbortWithErr(c, http.StatusInternalServerError, bindErr, "Failed binding the rule to its sidecars: %v", bindErr)
		return
	}
	switch err {
	case models.ErrAlreadyExists, sidecarbind.ErrBindingsMoved:
		c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
	case models.ErrNotFound:
		c.JSON(http.StatusBadRequest, gin.H{"message": "connection not found: a connection reference in the connection_ids field does not exist"})
	case nil:
		rule.Attributes = req.Attributes
		out := toOpenApi(rule)
		// The response type embeds the request, so this field is the optional
		// pointer. Always set on a read-back: the rule's real bindings, which
		// is what a round-trip must return whatever the write said.
		bound, loadErr := sidecarbind.Load(models.DB, ctx.GetOrgID(), services.SidecarRuleMask, rule.Name)
		if loadErr != nil {
			httputils.AbortWithErr(c, http.StatusInternalServerError, loadErr, "the rule was saved, but reading its sidecar targets failed: %v", loadErr)
			return
		}
		out.SidecarTargets = &bound
		c.JSON(http.StatusCreated, out)
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "Failed creating data masking rule: %v", err)
	}
}

// UpdateDataMaskingRule
//
//	@Summary		Update Data Masking Rule
//	@Description	Update Data Masking Rule
//	@Tags			Data Masking Rules
//	@Accept			json
//	@Produce		json
//	@Param			request			body		openapi.DataMaskingRuleRequest	true	"The request body resource"
//	@Success		200				{object}	openapi.DataMaskingRule
//	@Failure		400,404,409,422,500	{object}	openapi.HTTPError
//	@Router			/datamasking-rules/{id} [put]
func Put(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	req, payload := parseRequestPayload(c)
	if req == nil {
		return
	}

	ruleID := c.Param("id")
	existing, err := models.GetDataMaskingRuleByID(ctx.GetOrgID(), ruleID)
	switch err {
	case models.ErrNotFound:
		c.JSON(http.StatusNotFound, gin.H{"message": "resource not found"})
		return
	case nil:
		if existing.ManagedBy != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "this rule is managed by Hoop and cannot be modified directly"})
			return
		}
		if featureflag.IsEnabled(ctx.GetOrgID(), services.RulepackFlagName) && existing.RulepackID.Valid {
			c.JSON(http.StatusBadRequest, gin.H{"message": "this rule is owned by a rulepack and cannot be modified directly"})
			return
		}
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed fetching data masking rule: %v", err)
		return
	}

	licenseType := getLicenseType(ctx)
	if licenseType == license.OSSType {
		if err := validateOssRulesLimitations(req); err != nil {
			c.JSON(http.StatusForbidden, gin.H{"message": err.Error()})
			return
		}
	}

	supportedEntityTypes := payload.SupportedEntityTypes
	customEntityTypes := payload.CustomEntityTypes

	// The sidecar block this write leaves on the rule, which is what the gate
	// checks and what the row stores. A request that says nothing about it
	// keeps the stored one rather than clearing it, so an edit to the
	// entity types or the connections does not silently disarm a bound rule.
	bind := sidecarbind.Request{
		Kind: services.SidecarRuleMask, Name: req.Name, StoredName: existing.Name,
		Spec: req.SidecarSpec, StoredSpec: existing.SidecarSpec, Targets: req.SidecarTargets,
	}
	if !requireRedactProvider(c, req, bind.EffectiveSpec()) {
		return
	}
	if sidecarbind.Refuse(c, ctx.GetOrgID(), bind) {
		return
	}

	// An edit that turns an uncounted default into the admin's own rule must
	// fit the limit, as a new rule must.
	if licenseType == license.OSSType && services.IsUnchangedDefaultMask(existing) &&
		!services.IsUnchangedDefaultMask(&models.DataMaskingRule{
			Name: req.Name, SidecarSpec: bind.EffectiveSpec(), ScoreThreshold: req.ScoreThreshold,
			SupportedEntityTypes: supportedEntityTypes, CustomEntityTypes: customEntityTypes,
		}) {
		counted, err := CountedOSSRules(ctx.GetOrgID(), existing.ID)
		if err != nil {
			httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed listing data masking rules: %v", err)
			return
		}
		if counted >= 1 {
			c.JSON(http.StatusForbidden, gin.H{"message": "data masking rules are limited to 1 rule in OSS version"})
			return
		}
	}

	evt := audit.NewEvent(audit.ResourceDataMasking, audit.ActionUpdate).
		Resource(ruleID, req.Name).
		Set("name", req.Name).
		Set("description", req.Description).
		Set("supported_entity_types", supportedEntityTypes).
		Set("custom_entity_types", customEntityTypes).
		Set("score_threshold", req.ScoreThreshold).
		Set("connection_ids", req.ConnectionIDs).
		Set("attributes", req.Attributes)
	defer func() { evt.Log(c) }()

	rule := &models.DataMaskingRule{
		ID:                   ruleID,
		OrgID:                ctx.GetOrgID(),
		Name:                 req.Name,
		Description:          req.Description,
		SupportedEntityTypes: supportedEntityTypes,
		CustomEntityTypes:    customEntityTypes,
		ScoreThreshold:       req.ScoreThreshold,
		SidecarSpec:          bind.EffectiveSpec(),
		RulepackID:           existing.RulepackID,
		ConnectionIDs:        req.ConnectionIDs,
		UpdatedAt:            time.Now().UTC(),
	}
	var attrErr, bindErr error
	err = sidecarbind.Transaction(models.DB, func(tx *gorm.DB) error {
		// UpdateDataMaskingRuleTx fills an empty name from the row.
		attrErr, bindErr, rule.Name = nil, nil, req.Name
		// The sidecars' rows, then the mask lock: the lock order
		// (services.maskLockTx).
		if err := sidecarbind.LockMaskRuleTx(tx, ctx.GetOrgID(), existing.ID, req.SidecarTargets, req.ConnectionIDs); err != nil {
			return err
		}
		if err := models.UpdateDataMaskingRuleTx(tx, rule); err != nil {
			return err
		}
		if attrErr = upsertDatamaskingRuleAttributes(tx, ctx, req.Name, req.Attributes); attrErr != nil {
			return attrErr
		}
		bindErr = sidecarbind.PersistTx(tx, ctx.GetOrgID(), services.SidecarRuleMask, rule.Name, req.SidecarTargets)
		return bindErr
	})
	evt.Err(err)
	switch {
	case attrErr != nil:
		httputils.AbortWithErr(c, http.StatusInternalServerError, attrErr, "Failed upserting data masking rule attributes: %v", attrErr)
		return
	case bindErr != nil && services.IsBindingRefusal(bindErr):
		c.JSON(http.StatusUnprocessableEntity, gin.H{"message": bindErr.Error()})
		return
	case bindErr != nil:
		httputils.AbortWithErr(c, http.StatusInternalServerError, bindErr, "Failed binding the rule to its sidecars: %v", bindErr)
		return
	}
	switch err {
	case models.ErrNotFound:
		c.JSON(http.StatusNotFound, gin.H{"message": err.Error()})
	case models.ErrAlreadyExists, sidecarbind.ErrBindingsMoved:
		c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
	case nil:
		rule.Attributes = req.Attributes
		out := toOpenApi(rule)
		bound, loadErr := sidecarbind.Load(models.DB, ctx.GetOrgID(), services.SidecarRuleMask, rule.Name)
		if loadErr != nil {
			httputils.AbortWithErr(c, http.StatusInternalServerError, loadErr, "the rule was saved, but reading its sidecar targets failed: %v", loadErr)
			return
		}
		out.SidecarTargets = &bound
		c.JSON(http.StatusOK, out)
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "Failed updating data masking rule: %v", err)
	}
}

// ListDataMaskingRules
//
//	@Summary		List Data Masking Rules
//	@Description	List Data Masking Rules
//	@Tags			Data Masking Rules
//	@Accept			json
//	@Produce		json
//	@Success		200	{array}		openapi.DataMaskingRule
//	@Failure		500	{object}	openapi.HTTPError
//	@Router			/datamasking-rules [get]
func List(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	ruleList, err := models.ListDataMaskingRules(ctx.GetOrgID())
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed listing data masking rules: %v", err)
		return
	}
	// The web app reads the targets to show which traffic the rule protects.
	targets, err := sidecarbind.LoadAll(models.DB, ctx.GetOrgID(), services.SidecarRuleMask)
	if err != nil {
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed reading the sidecar targets of the rules: %v", err)
		return
	}

	rules := []openapi.DataMaskingRule{}
	for _, rule := range ruleList {
		out := toOpenApi(&rule)
		if bound, ok := targets[rule.Name]; ok {
			out.SidecarTargets = &bound
		}
		rules = append(rules, *out)
	}
	c.JSON(http.StatusOK, rules)
}

// GetDataMaskingRule
//
//	@Summary		Get Data Masking Rule
//	@Description	Get Data Masking Rule
//	@Tags			Data Masking Rules
//	@Accept			json
//	@Produce		json
//	@Param			id			path		string	true	"The unique identifier of the resource"
//	@Success		200			{object}	openapi.DataMaskingRule
//	@Failure		400,404,500	{object}	openapi.HTTPError
//	@Router			/datamasking-rules/{id} [get]
func Get(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	rule, err := models.GetDataMaskingRuleByID(ctx.GetOrgID(), c.Param("id"))
	switch err {
	case models.ErrNotFound:
		c.JSON(http.StatusNotFound, gin.H{"message": "resource not found"})
	case nil:
		out := toOpenApi(rule)
		// Read back on the single-rule route, which is what the edit form
		// loads. Without it the form opens with the picker empty and the next
		// save unbinds the rule from every sidecar it reached, so a failed
		// read answers 500 rather than a rule bound nowhere.
		bound, loadErr := sidecarbind.Load(models.DB, ctx.GetOrgID(), services.SidecarRuleMask, rule.Name)
		if loadErr != nil {
			httputils.AbortWithErr(c, http.StatusInternalServerError, loadErr, "failed reading the sidecar targets of the rule")
			return
		}
		out.SidecarTargets = &bound
		c.JSON(http.StatusOK, out)
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed fetching data masking rule: %v", err)
	}
}

// DeleteDataMaskingRule
//
//	@Summary		Delete Data Masking Rule
//	@Description	Delete a Data Masking Rule resource.
//	@Tags			Data Masking Rules
//	@Produce		json
//	@Param			id	path	string	true	"The unique identifier of the resource"
//	@Success		204
//	@Failure		404,409,500	{object}	openapi.HTTPError
//	@Router			/datamasking-rules/{id} [delete]
func Delete(c *gin.Context) {
	ctx := storagev2.ParseContext(c)
	ruleID := c.Param("id")
	existing, gerr := models.GetDataMaskingRuleByID(ctx.GetOrgID(), ruleID)
	switch gerr {
	case models.ErrNotFound:
		c.JSON(http.StatusNotFound, gin.H{"message": "resource not found"})
		return
	case nil:
		if existing.ManagedBy != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "this rule is managed by Hoop and cannot be deleted directly"})
			return
		}
		if featureflag.IsEnabled(ctx.GetOrgID(), services.RulepackFlagName) && existing.RulepackID.Valid {
			c.JSON(http.StatusBadRequest, gin.H{"message": "this rule is owned by a rulepack and cannot be deleted directly"})
			return
		}
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, gerr, "failed fetching data masking rule: %v", gerr)
		return
	}
	evt := audit.NewEvent(audit.ResourceDataMasking, audit.ActionDelete).
		Resource(ruleID, "")
	defer func() { evt.Log(c) }()

	// Under the mask lock, after the rows of its sidecars: a sidecar write
	// that binds or unbinds this rule as a default holds both
	// (services.maskLockTx).
	err := sidecarbind.Transaction(models.DB, func(tx *gorm.DB) error {
		if err := sidecarbind.LockMaskRuleTx(tx, ctx.GetOrgID(), ruleID, nil, nil); err != nil {
			return err
		}
		return models.DeleteDataMaskingRuleTx(tx, ctx.GetOrgID(), ruleID)
	})
	evt.Err(err)
	switch err {
	case models.ErrNotFound:
		c.JSON(http.StatusNotFound, gin.H{"message": "resource not found"})
	case sidecarbind.ErrBindingsMoved:
		c.JSON(http.StatusConflict, gin.H{"message": err.Error()})
	case nil:
		c.Writer.WriteHeader(http.StatusNoContent)
	default:
		httputils.AbortWithErr(c, http.StatusInternalServerError, err, "failed removing data masking rule: %v", err)
	}
}

func toOpenApi(obj *models.DataMaskingRule) *openapi.DataMaskingRule {
	entityTypes := []openapi.SupportedEntityTypesEntry{}
	for _, entry := range obj.SupportedEntityTypes {
		entityTypes = append(entityTypes, openapi.SupportedEntityTypesEntry{
			Name:        entry.Name,
			EntityTypes: entry.EntityTypes,
		})
	}
	customEntityTypes := []openapi.CustomEntityTypesEntry{}
	for _, entry := range obj.CustomEntityTypes {
		customEntityTypes = append(customEntityTypes, openapi.CustomEntityTypesEntry{
			Name:     entry.Name,
			Regex:    entry.Regex,
			DenyList: entry.DenyList,
			Score:    entry.Score,
		})
	}

	return &openapi.DataMaskingRule{
		ID:             obj.ID,
		ManagedBy:      obj.ManagedBy,
		CatalogDefault: services.IsUnchangedDefaultMask(obj),
		SidecarDefault: services.IsUnchangedDefaultSidecar(obj),
		DataMaskingRuleRequest: openapi.DataMaskingRuleRequest{
			Name:                    obj.Name,
			Description:             obj.Description,
			SupportedEntityTypes:    entityTypes,
			CustomEntityTypesEntrys: customEntityTypes,
			ScoreThreshold:          obj.ScoreThreshold,
			SidecarSpec:             obj.SidecarSpec,
			ConnectionIDs:           obj.ConnectionIDs,
			Attributes:              obj.Attributes,
			UpdatedAt:               obj.UpdatedAt,
		},
	}
}

func upsertDatamaskingRuleAttributes(db *gorm.DB, ctx *storagev2.Context, ruleName string, attributeNames []string) error {
	orgID := uuid.MustParse(ctx.GetOrgID())
	return models.UpsertDatamaskingRuleAttributes(db, orgID, ruleName, attributeNames)
}

// parseRequestPayload parses the openapi-shaped HTTP body and validates it
// through the same model-shaped contract used by the MCP server. The returned
// RulePayload is also the persistence shape, avoiding a second conversion.
func parseRequestPayload(c *gin.Context) (*openapi.DataMaskingRuleRequest, RulePayload) {
	req := openapi.DataMaskingRuleRequest{}
	if err := c.ShouldBindJSON(&req); err != nil {
		log.Errorf("failed parsing request payload, err=%v", err)
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return nil, RulePayload{}
	}
	payload := rulePayloadFromRequest(&req)
	if err := ValidateRulePayload(payload); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
		return nil, RulePayload{}
	}
	return &req, payload
}
